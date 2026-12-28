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
	msg := formatUpdateError(err, stageCheck, "v2.6.0", ChannelRC)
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
		Check: func(context.Context, Channel) (*Release, error) {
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
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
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
		Check: func(context.Context, Channel) (*Release, error) {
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
		u.beginCheck(checkAutomatic)
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	if installs.Load() != 1 {
		t.Fatalf("expected 1 auto-install, got %d", installs.Load())
	}
}

func TestFallbackCheckForReadOnlyInstall(t *testing.T) {
	t.Parallel()
	var chSeen atomic.Value
	h := newHarness(t, Deps{
		Enabled:        func() bool { return false }, // e.g. Linux .deb in /opt
		CurrentVersion: func() string { return "2.1.2" },
		SetChannel:     func(ch Channel) { chSeen.Store(ch) },
		CheckFallback: func(_ context.Context, current string, ch Channel) (*Release, error) {
			if current != "v2.1.2" || ch != ChannelRC {
				return nil, fmt.Errorf("unexpected args current=%q ch=%q", current, ch)
			}
			return &Release{Version: "2.2.0-rc.1", ReleaseURL: "https://example.test/rc1"}, nil
		},
	})

	h.onUI(func(u *Updater) {
		if u.CanInstall || !u.CanCheck() {
			t.Fatalf("expected read-only check capability: CanInstall=%v CanCheck=%v", u.CanInstall, u.CanCheck())
		}
		u.ApplyPreferences(Preferences{Channel: ChannelRC})
		u.CheckNow()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
	h.onUI(func(u *Updater) {
		if got, _ := chSeen.Load().(Channel); got != ChannelRC {
			t.Fatalf("SetChannel got %q, want rc", got)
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
	var cancelled atomic.Bool
	installStarted := make(chan struct{}, 1)
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		FirstDelay:     5 * time.Millisecond,
		CheckInterval:  10 * time.Millisecond,
		Check: func(context.Context, Channel) (*Release, error) {
			if !cancelled.Load() {
				return &Release{
					Version: "2.2.0",
					Install: func(ctx context.Context, _ func(int64, int64)) error {
						installStarted <- struct{}{}
						<-ctx.Done()
						cancelled.Store(true)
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
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseUpToDate && cancelled.Load() })
}

func TestDevBuildSkipsChecksAndExplainsOnManualCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Deps{
		Enabled:        func() bool { return false },
		CurrentVersion: func() string { return "dev" },
		CheckFallback: func(context.Context, string, Channel) (*Release, error) {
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
		Check: func(context.Context, Channel) (*Release, error) {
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
		Check: func(context.Context, Channel) (*Release, error) {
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

func TestMainVersionParsingDisplayAndLinks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ver       string
		wantOK    bool
		wantSHA   string
		wantLabel string
		wantCh    Channel
	}{
		{"2.8.2-main.763.g4da745a4", true, "4da745a4", "Main · 4da745a4", ChannelMain},
		{"v2.8.2-rc.1.main.766.g560fe9bf", true, "560fe9bf", "Main · 560fe9bf", ChannelMain},
		{"2.8.2-rc.1.main.766.g560fe9bf3f716754e86d02e66f9d1f2c15f402c6", true, "560fe9bf3f716754e86d02e66f9d1f2c15f402c6", "Main · 560fe9bf", ChannelMain},
		{"2.8.2-rc.1", false, "", "v2.8.2-rc.1", ChannelRC},
		{"2.8.2", false, "", "v2.8.2", ChannelStable},
		{"dev", false, "", "dev", ""},
		{"v2.8.2-3-g601edd34", false, "", "v2.8.2-3-g601edd34", ""},
	}
	for _, tc := range cases {
		sha, ok := ParseMainVersion(tc.ver)
		if ok != tc.wantOK || sha != tc.wantSHA {
			t.Errorf("ParseMainVersion(%q) = (%q, %v), want (%q, %v)", tc.ver, sha, ok, tc.wantSHA, tc.wantOK)
		}
		if got := DisplayLabel(tc.ver); got != tc.wantLabel {
			t.Errorf("DisplayLabel(%q) = %q, want %q", tc.ver, got, tc.wantLabel)
		}
		if got := VersionChannel(tc.ver); got != tc.wantCh {
			t.Errorf("VersionChannel(%q) = %q, want %q", tc.ver, got, tc.wantCh)
		}
		if tc.wantOK {
			u := ReleaseURL("org/app", tc.ver)
			if strings.Contains(u, "/releases/tag/") || !strings.Contains(u, "/commit/"+tc.wantSHA) {
				t.Errorf("ReleaseURL(%q) = %q, must link to commit and never fabricate /releases/tag/", tc.ver, u)
			}
		}
	}
	// Semver ordering between Main, RC, and Stable.
	if CompareVersions("2.8.2-main.763.g4da745a4", "2.8.2-rc.1") >= 0 {
		t.Fatal("2.8.2-main.763 should sort before 2.8.2-rc.1")
	}
	if CompareVersions("2.8.2-rc.1.main.766.g560fe9bf", "2.8.2-rc.1") <= 0 {
		t.Fatal("2.8.2-rc.1.main.766 should sort after 2.8.2-rc.1")
	}
	if CompareVersions("2.8.2-rc.1.main.766.g560fe9bf", "2.8.2") >= 0 {
		t.Fatal("2.8.2-rc.1.main.766 should sort before 2.8.2")
	}
}

func TestCheckIntervalForChannel(t *testing.T) {
	t.Parallel()
	if got := CheckIntervalForChannel(ChannelMain); got != 15*time.Minute {
		t.Fatalf("Main interval = %v, want 15m", got)
	}
	if got := CheckIntervalForChannel(ChannelRC); got != 30*time.Minute {
		t.Fatalf("RC interval = %v, want 30m", got)
	}
	if got := CheckIntervalForChannel(ChannelStable); got != 120*time.Minute {
		t.Fatalf("Stable interval = %v, want 120m", got)
	}
}

func TestMainUpdateSourceManifestAndAbsoluteDownloadURL(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates/desktop/main/update-linux-amd64.json":
			fmt.Fprintf(w, `{"version":"2.8.2-rc.1.main.766.g560fe9bf","url":"%s/updates/desktop/builds/560fe9bf/amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz","size":5}`, srv.URL)
		case "/updates/desktop/builds/560fe9bf/amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz":
			fmt.Fprint(w, "hello")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := newMainUpdateSource(srv.URL+"/updates/desktop/main", "linux", "amd64", srv.Client().Transport)
	slot := &feedVersionSlot{}
	ctx := withFeedVersionSlot(context.Background(), slot)
	rc, err := src.Manifest(ctx, false)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), "2.8.2-rc.1.main.766.g560fe9bf") {
		t.Fatalf("manifest body = %q, err=%v", string(body), err)
	}
	if got := slot.get(); got != "2.8.2-rc.1.main.766.g560fe9bf" {
		t.Fatalf("recorded feed version = %q", got)
	}

	dl, err := src.Open(context.Background(), srv.URL+"/updates/desktop/builds/560fe9bf/amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	b, err := io.ReadAll(dl)
	dl.Close()
	if err != nil || string(b) != "hello" {
		t.Fatalf("archive = %q, err=%v", string(b), err)
	}

	if _, err := src.Open(context.Background(), "http://amdl.dev/insecure.tar.gz"); err == nil || !strings.Contains(err.Error(), "updates need HTTPS") {
		t.Fatalf("expected HTTPS rejection, got %v", err)
	}
}

func TestCheckMainManifestReadOnlyAndReusedRelease(t *testing.T) {
	t.Parallel()
	var githubHits atomic.Int32
	var manifestBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates/desktop/main/update-linux-amd64.json":
			fmt.Fprint(w, manifestBody.Load().(string))
		case "/repos/org/app/releases/tags/v2.8.2":
			githubHits.Add(1)
			fmt.Fprint(w, `{"tag_name":"v2.8.2","html_url":"https://github.com/org/app/releases/tag/v2.8.2","body":"<!-- amdl-release: {\"schema\":1,\"version\":\"v2.8.2\",\"level\":\"breaking\",\"auto_install\":false} -->\n## English\n\n### Breaking Changes\n\n- Changed schema."}`)
		default:
			if strings.HasPrefix(r.URL.Path, "/repos/") {
				githubHits.Add(1)
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Main synthetic build: returns direct DownloadURL + CommitURL, empty ReleaseURL, ZERO GitHub API calls.
	dlMain := srv.URL + "/updates/desktop/builds/560fe9bf/amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz"
	manifestBody.Store(fmt.Sprintf(`{"version":"2.8.2-rc.1.main.766.g560fe9bf","date":"2026-12-27T12:00:00Z","url":%q,"size":1024}`, dlMain))
	rel, err := CheckMainManifestForTarget(context.Background(), srv.Client(), srv.URL+"/updates/desktop/main", srv.URL, "org/app", "v2.8.2-rc.1", "linux", "amd64")
	if err != nil || rel == nil {
		t.Fatalf("main manifest check: rel=%+v err=%v", rel, err)
	}
	if rel.Version != "2.8.2-rc.1.main.766.g560fe9bf" || rel.DownloadURL != dlMain {
		t.Fatalf("unexpected main release: %+v", rel)
	}
	if rel.ReleaseURL != "" || rel.CommitURL != "https://github.com/org/app/commit/560fe9bf" {
		t.Fatalf("main release URLs wrong: release=%q commit=%q", rel.ReleaseURL, rel.CommitURL)
	}
	if githubHits.Load() != 0 {
		t.Fatalf("must not query GitHub for synthetic main version, got %d hits", githubHits.Load())
	}

	// 2. Main feed reuses official Stable release v2.8.2: keeps real ReleaseURL, DownloadURL, and fetches GitHub notes (preserving breaking gate).
	dlStable := srv.URL + "/org/app/releases/download/v2.8.2/amdl-desktop-2.8.2-linux-amd64.tar.gz"
	manifestBody.Store(fmt.Sprintf(`{"version":"2.8.2","date":"2026-12-27T12:00:00Z","url":%q,"size":2048}`, dlStable))
	rel, err = CheckMainManifestForTarget(context.Background(), srv.Client(), srv.URL+"/updates/desktop/main", srv.URL, "org/app", "v2.8.2-rc.1.main.766.g560fe9bf", "linux", "amd64")
	if err != nil || rel == nil {
		t.Fatalf("reused stable manifest check: rel=%+v err=%v", rel, err)
	}
	if rel.Version != "2.8.2" || rel.DownloadURL != dlStable || rel.ReleaseURL != "https://github.com/org/app/releases/tag/v2.8.2" {
		t.Fatalf("unexpected reused release: %+v", rel)
	}
	if !rel.RequiresManualInstall() || rel.EffectiveLevel() != LevelBreaking {
		t.Fatalf("reused breaking release lost breaking gate: level=%v manual=%v", rel.EffectiveLevel(), rel.RequiresManualInstall())
	}
	if githubHits.Load() != 1 {
		t.Fatalf("expected 1 GitHub notes fetch for reused official release, got %d", githubHits.Load())
	}

	// 3. No downgrade when current is already newer than Main manifest.
	slot := &feedVersionSlot{}
	rel, err = CheckMainManifestForTarget(withFeedVersionSlot(context.Background(), slot), srv.Client(), srv.URL+"/updates/desktop/main", srv.URL, "org/app", "v2.9.0", "linux", "amd64")
	if err != nil || rel != nil {
		t.Fatalf("expected nil (no downgrade), got rel=%+v err=%v", rel, err)
	}
	if slot.get() != "2.8.2" {
		t.Fatalf("expected recorded feed version 2.8.2, got %q", slot.get())
	}
}

func TestCheckGitHubReleaseReadOnlyIncludesDirectDownloadURL(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/org/app/releases/latest" {
			fmt.Fprintf(w, `{
				"tag_name": "v2.8.2",
				"html_url": "https://github.com/org/app/releases/tag/v2.8.2",
				"assets": [
					{"name": "amdl-desktop_2.8.2_amd64.deb", "browser_download_url": "%s/org/app/releases/download/v2.8.2/amdl-desktop_2.8.2_amd64.deb"},
					{"name": "amdl-desktop-2.8.2-linux-amd64.tar.gz", "browser_download_url": "%s/org/app/releases/download/v2.8.2/amdl-desktop-2.8.2-linux-amd64.tar.gz"}
				]
			}`, srv.URL, srv.URL)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rel, err := CheckGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, "org/app", "v2.8.1", false, "linux", "amd64")
	if err != nil || rel == nil {
		t.Fatalf("CheckGitHubReleaseForTarget: rel=%+v err=%v", rel, err)
	}
	wantDL := srv.URL + "/org/app/releases/download/v2.8.2/amdl-desktop_2.8.2_amd64.deb"
	if rel.DownloadURL != wantDL {
		t.Fatalf("DownloadURL = %q, want %q", rel.DownloadURL, wantDL)
	}
}

func TestChannelSwitchCancelsInFlightCheckAndDropsStaleResponse(t *testing.T) {
	t.Parallel()
	started := make(chan Channel, 2)
	canceled := make(chan Channel, 2)
	releaseStale := make(chan struct{})

	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "linux",
		GOARCH:         "amd64",
		Check: func(ctx context.Context, ch Channel) (*Release, error) {
			started <- ch
			if ch == ChannelStable {
				<-ctx.Done()
				canceled <- ch
				<-releaseStale
				// Return a stale response even after ctx cancel to verify opGen drops it.
				return &Release{Version: "2.8.2"}, nil
			}
			return &Release{
				Version:   "2.8.2-main.763.g4da745a4",
				CommitURL: "https://github.com/AMDL-Web/apple-music-downloader/commit/4da745a4",
				Install:   func(context.Context, func(int64, int64)) error { return nil },
			}, nil
		},
	})

	h.onUI(func(u *Updater) { u.CheckNow() })
	if ch := <-started; ch != ChannelStable {
		t.Fatalf("first check channel = %q, want stable", ch)
	}

	// Switch to Main while Stable check is in-flight: must cancel Stable check and reset to idle.
	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{Channel: ChannelMain})
		if u.State != PhaseIdle || u.Channel() != ChannelMain {
			t.Fatalf("after switch: state=%v channel=%q", u.State, u.Channel())
		}
	})
	if ch := <-canceled; ch != ChannelStable {
		t.Fatalf("canceled channel = %q, want stable", ch)
	}
	close(releaseStale)

	// New check on Main returns the Main build and is never clobbered by stale Stable result.
	h.onUI(func(u *Updater) { u.CheckNow() })
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
	h.onUI(func(u *Updater) {
		if u.Available == nil || u.Available.Version != "2.8.2-main.763.g4da745a4" {
			t.Fatalf("unexpected available release: %+v", u.Available)
		}
		if u.Available.ReleaseURL != "" || !strings.Contains(u.Available.CommitURL, "/commit/4da745a4") {
			t.Fatalf("main release URLs wrong: %+v", u.Available)
		}
	})
}

func TestChannelSwitchBlockedWhileDownloadingOrReadyToRestart(t *testing.T) {
	t.Parallel()
	installStarted := make(chan struct{}, 1)
	finishInstall := make(chan struct{})
	var channelSets []Channel
	var mu sync.Mutex

	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "darwin",
		GOARCH:         "arm64",
		SetChannel: func(ch Channel) {
			mu.Lock()
			channelSets = append(channelSets, ch)
			mu.Unlock()
		},
		Check: func(context.Context, Channel) (*Release, error) {
			return &Release{
				Version: "2.8.2",
				Install: func(_ context.Context, _ func(int64, int64)) error {
					installStarted <- struct{}{}
					<-finishInstall
					return nil
				},
			}, nil
		},
	})

	h.onUI(func(u *Updater) { u.CheckNow() })
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })

	h.onUI(func(u *Updater) { u.Install() })
	<-installStarted
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseDownloading })

	// Attempt to switch to Main while downloading -> must be rejected.
	h.onUI(func(u *Updater) {
		if u.CanSwitchChannel() {
			t.Fatal("CanSwitchChannel should be false while downloading")
		}
		u.ApplyPreferences(Preferences{Channel: ChannelMain})
		if u.Channel() != ChannelStable || u.State != PhaseDownloading {
			t.Fatalf("channel switch leaked during download: ch=%q state=%v", u.Channel(), u.State)
		}
	})

	close(finishInstall)
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })

	// Attempt to switch to RC while ready to restart -> must be rejected.
	h.onUI(func(u *Updater) {
		if u.CanSwitchChannel() {
			t.Fatal("CanSwitchChannel should be false while ready to restart")
		}
		u.ApplyPreferences(Preferences{Channel: ChannelRC})
		if u.Channel() != ChannelStable || u.State != PhaseReadyToRestart {
			t.Fatalf("channel switch leaked while ready to restart: ch=%q state=%v", u.Channel(), u.State)
		}
	})
}

func TestWaitingForLowerChannelAndUnsupportedMainGuard(t *testing.T) {
	t.Parallel()

	// Running a Main build but subscribed to Stable: must show WaitingForChannel without downgrading.
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.2-main.763.g4da745a4" },
		GOOS:           "darwin",
		GOARCH:         "arm64",
		Check: func(ctx context.Context, _ Channel) (*Release, error) {
			recordFeedVersion(ctx, "2.8.1")
			return nil, nil
		},
	})
	h.onUI(func(u *Updater) {
		if !u.SupportsMain() {
			t.Fatal("darwin/arm64 should support Main")
		}
		if u.CurrentCommitURL() != "https://github.com/AMDL-Web/apple-music-downloader/commit/4da745a4" {
			t.Fatalf("CurrentCommitURL = %q", u.CurrentCommitURL())
		}
		if !u.WaitingForChannel() {
			t.Fatal("running Main while subscribed to Stable should report WaitingForChannel")
		}
		u.CheckNow()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseUpToDate })
	h.onUI(func(u *Updater) {
		if !u.WaitingForChannel() || u.TargetVersion != "2.8.1" {
			t.Fatalf("after check: waiting=%v target=%q", u.WaitingForChannel(), u.TargetVersion)
		}
		// Switching back to Main clears WaitingForChannel (since running build IS Main).
		u.ApplyPreferences(Preferences{Channel: ChannelMain})
		if u.WaitingForChannel() {
			t.Fatal("running Main while subscribed to Main should not report WaitingForChannel")
		}
	})

	// Unsupported target (windows/amd64) hides and clamps Main to Stable.
	hWin := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "windows",
		GOARCH:         "amd64",
	})
	hWin.onUI(func(u *Updater) {
		if u.SupportsMain() {
			t.Fatal("windows/amd64 must not support Main")
		}
		u.ApplyPreferences(Preferences{Channel: ChannelMain})
		if u.Channel() != ChannelStable {
			t.Fatalf("windows/amd64 channel = %q, want stable", u.Channel())
		}
	})
}

func TestCancelAfterInstallCompletedPreservesRestart(t *testing.T) {
	t.Parallel()
	posted := make(chan func(), 1)
	release := Release{
		Version: "2.8.2-rc.1",
		Install: func(context.Context, func(int64, int64)) error { return nil },
	}
	u := New(func(fn func()) { posted <- fn }, Deps{
		Enabled: func() bool { return true },
		Check: func(context.Context, Channel) (*Release, error) {
			fresh := release
			return &fresh, nil
		},
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(Preferences{Channel: ChannelRC})
	u.State, u.Available = PhaseAvailable, &release
	u.Install()
	(<-posted)()       // Deliver the fresh manifest to start installation.
	finish := <-posted // The install committed, but the UI has not yet received the result.
	u.Cancel()
	u.ApplyPreferences(Preferences{Channel: ChannelStable})
	finish()
	if u.Installed != "2.8.2-rc.1" || u.State != PhaseReadyToRestart || u.Channel() != ChannelRC || u.CanSwitchChannel() {
		t.Fatalf("lost completed install: installed=%q state=%v channel=%v", u.Installed, u.State, u.Channel())
	}
}

func TestInstallRefreshesStalePromptOnSelectedChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel        Channel
		prompt, latest string
	}{
		{ChannelStable, "2.8.1", "2.8.5"},
		{ChannelRC, "2.8.1-rc.1", "2.8.1-rc.10"},
		{ChannelMain, "2.8.1-rc.1.main.101.gabcdef1", "2.8.1-rc.1.main.120.gabcdef2"},
	} {
		t.Run(string(tc.channel), func(t *testing.T) {
			t.Parallel()
			var checks, installs atomic.Int32
			h := newHarness(t, Deps{
				Enabled:        func() bool { return true },
				CurrentVersion: func() string { return "2.8.0" },
				GOOS:           "linux",
				GOARCH:         "amd64",
				Check: func(_ context.Context, ch Channel) (*Release, error) {
					if ch != tc.channel {
						t.Errorf("checked %s, want %s", ch, tc.channel)
					}
					version := tc.latest
					if checks.Add(1) == 1 {
						version = tc.prompt
					}
					return &Release{Version: version, Install: func(context.Context, func(int64, int64)) error {
						installs.Add(1)
						if version != tc.latest {
							t.Errorf("installed stale package %s, want %s", version, tc.latest)
						}
						return nil
					}}, nil
				},
			})
			h.onUI(func(u *Updater) {
				u.ApplyPreferences(Preferences{Channel: tc.channel})
				u.CheckNow()
			})
			h.waitFor(t, func(u *Updater) bool { return u.HasPrompt() })
			h.onUI(func(u *Updater) {
				u.Install()
				u.Install()
			})
			h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
			h.onUI(func(u *Updater) {
				if installs.Load() != 1 || checks.Load() != 2 || u.Installed != tc.latest || u.Available.Version != tc.latest || u.TargetVersion != tc.latest {
					t.Fatalf("checks=%d installs=%d installed=%q available=%q target=%q", checks.Load(), installs.Load(), u.Installed, u.Available.Version, u.TargetVersion)
				}
			})
		})
	}
}

func TestInstallRefreshGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		version, notes, skipped string
		err                     error
		want                    Phase
	}{
		{name: "withdrawn", want: PhaseUpToDate},
		{name: "offline", err: context.DeadlineExceeded, want: PhaseFailed},
		{name: "skipped", version: "2.9.0", skipped: "v2.9.0", want: PhaseAvailable},
		{name: "earlier", version: "2.8.1", want: PhaseAvailable},
		{name: "breaking", version: "3.0.0", notes: "## English\n\n### Breaking Changes\n\n- Removed legacy support.", want: PhaseAvailable},
		{name: "new manual requirement", version: "2.8.2", notes: `<!-- amdl-release: {"schema":1,"version":"v2.8.2","level":"standard","auto_install":false} -->`, want: PhaseAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var installs atomic.Int32
			install := func(context.Context, func(int64, int64)) error {
				installs.Add(1)
				return nil
			}
			h := newHarness(t, Deps{
				Enabled:        func() bool { return true },
				CurrentVersion: func() string { return "2.8.0" },
				Check: func(context.Context, Channel) (*Release, error) {
					if tc.version == "" {
						return nil, tc.err
					}
					return &Release{Version: tc.version, Notes: tc.notes, Install: install}, nil
				},
			})
			h.onUI(func(u *Updater) {
				u.ApplyPreferences(Preferences{AutoDownload: true, SkippedVersion: tc.skipped})
				u.State, u.Available = PhaseAvailable, &Release{Version: "2.8.2", Install: install}
				u.Install()
			})
			h.waitFor(t, func(u *Updater) bool { return u.State != PhaseChecking })
			h.onUI(func(u *Updater) {
				if u.State != tc.want || installs.Load() != 0 {
					t.Fatalf("phase=%v, installs=%d", u.State, installs.Load())
				}
				switch tc.want {
				case PhaseUpToDate:
					if u.Available != nil {
						t.Fatal("withdrawn update is still offered")
					}
				case PhaseFailed:
					if u.Err == "" || u.Available == nil {
						t.Fatal("refresh failure should explain the error and allow retry")
					}
				case PhaseAvailable:
					if u.Available.Version != tc.version || (tc.notes != "" && !u.AutoInstallBlocked) {
						t.Fatalf("available=%q blocked=%v", u.Available.Version, u.AutoInstallBlocked)
					}
				}
			})
		})
	}
}

func TestInstallRefreshDiscardsQueuedResult(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"cancel", "switch"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			posted := make(chan func(), 1)
			release := &Release{Version: "2.8.5", Install: func(context.Context, func(int64, int64)) error {
				t.Error("discarded refresh started an installation")
				return nil
			}}
			u := New(func(fn func()) { posted <- fn }, Deps{
				Enabled: func() bool { return true },
				Check:   func(context.Context, Channel) (*Release, error) { return release, nil },
			})
			t.Cleanup(u.Close)
			u.State, u.Available = PhaseAvailable, &Release{Version: "2.8.1", Install: release.Install}
			u.Install()
			finish := <-posted
			if action == "cancel" {
				u.Cancel()
				finish()
				if u.State != PhaseAvailable || u.Available.Version != "2.8.1" {
					t.Fatal("cancel did not preserve the original prompt")
				}
			} else {
				u.ApplyPreferences(Preferences{Channel: ChannelRC})
				finish()
				if u.State != PhaseIdle || u.Available != nil || u.Channel() != ChannelRC {
					t.Fatal("the previous channel's update survived a switch")
				}
			}
		})
	}
}

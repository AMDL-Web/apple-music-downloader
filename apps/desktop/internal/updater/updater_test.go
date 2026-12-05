package updater

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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

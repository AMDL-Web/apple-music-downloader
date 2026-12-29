package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func TestChannelSwitchUsesMonotonicSemVer(t *testing.T) {
	t.Parallel()
	// The pending package and the online Main head may both be ahead of RC.
	// Neither participates in the comparison.
	for _, tc := range []struct {
		from, to        Channel
		running, target string
		allow           bool
	}{
		{ChannelMain, ChannelRC, "2.8.2-rc.1.main.789.g79b896c4", "2.8.2-rc.2", true},
		{ChannelMain, ChannelStable, "2.8.2-main.106.g12345678", "2.8.2", true},
		{ChannelMain, ChannelStable, "2.8.2-main.106.g12345678", "2.8.1", false},
		{ChannelMain, ChannelRC, "2.8.2-rc.1.main.789.g79b896c4", "2.8.2-rc.1", false},
		{ChannelStable, ChannelMain, "2.8.1", "2.8.2-main.106.g12345678", true},
		{ChannelStable, ChannelRC, "2.8.1", "2.8.1-rc.1", false},
		{ChannelRC, ChannelStable, "2.8.1-rc.1", "2.8.1", true},
		{ChannelRC, ChannelMain, "2.8.2-rc.1", "2.8.2-rc.1.main.790.g55e90bde", true},
		{ChannelMain, ChannelRC, "2.8.2-main.106.g12345678", "dev", false},
	} {
		t.Run(string(tc.from)+"-"+string(tc.to)+"-"+tc.target, func(t *testing.T) {
			t.Parallel()
			old, next := &testPrepared{}, &testPrepared{}
			var saved Channel
			h := newHarness(t, Deps{
				GOOS: "linux", GOARCH: "amd64", Enabled: func() bool { return true }, CurrentVersion: func() string { return tc.running },
				Probe: func(ctx context.Context, current string, ch Channel) (*Release, error) {
					if ch != tc.to {
						t.Errorf("probed %s", ch)
					}
					if err := compareReleaseOrder(current, tc.target); err != nil {
						return nil, err
					}
					return stagedRelease(tc.target, next), nil
				},
			})
			h.onUI(func(u *Updater) {
				u.ApplyPreferences(Preferences{Channel: tc.from, AutoCheck: true, AutoDownload: true})
				u.Start()
				u.beginInstall(stagedRelease("2.8.2-main.795.g98765432", old))
			})
			h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
			h.onUI(func(u *Updater) {
				apply := func() { p := u.Prefs; p.Channel = tc.to; u.ApplyPreferences(p) }
				apply()
				if u.Channel() != tc.from {
					t.Fatal("unverified preference write bypassed the probe")
				}
				u.SwitchChannel(tc.to, func() { saved = tc.to; apply() })
			})
			h.waitFor(t, func(u *Updater) bool { return u.Switching == "" && u.State == PhaseReadyToRestart })
			h.onUI(func(u *Updater) {
				if tc.allow {
					if saved != tc.to || u.Channel() != tc.to || u.Installed != tc.target || old.discards != 1 || old.commits != 0 {
						t.Fatalf("saved=%s channel=%s ready=%s old=%+v", saved, u.Channel(), u.Installed, old)
					}
					if err := u.CommitPending(); err != nil || next.commits != 1 || old.commits != 0 {
						t.Fatalf("quit: %v old=%+v next=%+v", err, old, next)
					}
				} else if saved != "" || u.Channel() != tc.from || (u.ChannelError == "" && !u.ChannelOlder(tc.to)) || old.discards != 0 || u.Installed != "2.8.2-main.795.g98765432" {
					t.Fatalf("rejection lost pending update: %s %s %+v", u.Channel(), u.Installed, old)
				}
			})
		})
	}
}

func stagedRelease(version string, p Prepared) *Release {
	return &Release{Version: version, Prepare: func(context.Context, func(int64, int64)) (Prepared, error) { return p, nil }}
}

func TestCancelReadySkipsAutomaticRetry(t *testing.T) {
	t.Parallel()
	pending := &testPrepared{}
	var relaunched bool
	h := newHarness(t, Deps{Enabled: func() bool { return true }, Relaunch: func() { relaunched = true }})
	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{AutoCheck: true, AutoDownload: true})
		u.finishCheck(checkAutomatic, ChannelStable, stagedRelease("2.8.1", pending), "", nil)
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	h.onUI(func(u *Updater) {
		if skip := u.Cancel(); skip != "2.8.1" {
			t.Fatal(skip)
		}
		u.finishCheck(checkAutomatic, ChannelStable, stagedRelease("2.8.1", pending), "", nil)
		u.Restart()
		if u.HasPrompt() || u.State != PhaseAvailable || pending.discards != 1 || pending.commits != 0 || relaunched {
			t.Fatal("cancelled update came back")
		}
		u.finishCheck(checkAutomatic, ChannelStable, stagedRelease("2.8.2", &testPrepared{err: errors.New("locked")}), "", nil)
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	h.onUI(func(u *Updater) {
		u.Restart()
		if u.State != PhaseFailed || u.Err == "" || relaunched {
			t.Fatal("failed commit relaunched")
		}
	})
}

func TestChannelSwitchDuringDownload(t *testing.T) {
	t.Parallel()
	posted := make(chan func(), 4)
	downloading, canceled := make(chan struct{}), make(chan struct{})
	u := New(func(f func()) { posted <- f }, Deps{
		CurrentVersion: func() string { return "2.8.0" },
		Probe:          func(context.Context, string, Channel) (*Release, error) { return &Release{Version: "2.8.1-rc.1"}, nil },
	})
	defer u.Close()
	u.Start()
	u.beginInstall(&Release{Version: "2.8.1", Prepare: func(ctx context.Context, _ func(int64, int64)) (Prepared, error) {
		close(downloading)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}})
	<-downloading
	u.SwitchChannel(ChannelRC, func() { u.ApplyPreferences(Preferences{Channel: ChannelRC}) })
	(<-posted)()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("download kept running")
	}
	if u.State != PhaseAvailable || u.Available.Version != "2.8.1-rc.1" || u.Channel() != ChannelRC {
		t.Fatal("download clobbered new channel")
	}
}

func TestChannelRCSelectsHighestSemVer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"v2.8.2-rc.1","published_at":"2026-12-27T15:49:13Z"},{"tag_name":"v2.8.2-rc.2","published_at":"2026-12-27T10:00:00Z"}]`)
	}))
	defer srv.Close()
	r, err := CheckGitHubReleaseForTarget(t.Context(), srv.Client(), srv.URL, "org/app", "dev", true, "linux", "amd64")
	if err != nil || r == nil || r.Version != "2.8.2-rc.2" {
		t.Fatalf("unexpected candidate: %+v %v", r, err)
	}
}

func TestChannelReleaseSearchPaginatesByPlatform(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"tag_name":"v2.8.2-rc.1","published_at":"2026-12-27T15:49:13Z"},{"tag_name":"v2.8.2-rc.2","published_at":"2026-12-28T04:46:50Z"}]`)
			return
		}
		fmt.Fprint(w, "[")
		for i := range 20 {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprint(w, `{"tag_name":"v2.8.3-rc.1","assets":[{"name":"update-windows-amd64.json"}]}`)
		}
		fmt.Fprint(w, "]")
	}))
	defer srv.Close()
	r, err := CheckGitHubReleaseForTarget(t.Context(), srv.Client(), srv.URL, "org/app", "dev", true, "linux", "amd64")
	if err != nil || r == nil || r.Version != "2.8.2-rc.2" {
		t.Fatalf("release=%+v error=%v", r, err)
	}
}

func TestChannelSwitchReusesSameRelease(t *testing.T) {
	t.Parallel()
	pending, duplicate := &testPrepared{}, &testPrepared{}
	h := newHarness(t, Deps{
		CurrentVersion: func() string { return "2.8.0" },
		Enabled:        func() bool { return true },
		Probe: func(context.Context, string, Channel) (*Release, error) {
			return stagedRelease("2.8.1", duplicate), nil
		},
	})
	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{Channel: ChannelStable, AutoCheck: true, AutoDownload: true})
		u.Start()
		u.finishCheck(checkAutomatic, ChannelStable, stagedRelease("2.8.1", pending), "", nil)
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	h.onUI(func(u *Updater) {
		u.SwitchChannel(ChannelRC, func() { p := u.Prefs; p.Channel = ChannelRC; u.ApplyPreferences(p) })
	})
	h.waitFor(t, func(u *Updater) bool { return u.Channel() == ChannelRC && u.State == PhaseReadyToRestart })
	h.onUI(func(u *Updater) {
		if err := u.CommitPending(); err != nil || pending.commits != 1 || pending.discards != 0 || duplicate.commits != 0 {
			t.Fatalf("shared release downloaded again: %v original=%+v duplicate=%+v", err, pending, duplicate)
		}
	})
}

func TestChannelRCChoiceIsIndependentOfNewerStable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/app/releases.atom":
			fmt.Fprint(w, `<feed><entry><link href="https://github.com/org/app/releases/tag/v2.8.1"/></entry><entry><link href="https://github.com/org/app/releases/tag/v2.8.1-rc.1"/></entry></feed>`)
		case "/repos/org/app/releases":
			fmt.Fprint(w, `[{"tag_name":"v2.8.1"},{"tag_name":"v2.8.1-rc.1","prerelease":true}]`)
		case "/org/app/releases/download/v2.8.1-rc.1/update-linux-amd64.json":
			fmt.Fprint(w, `{"version":"2.8.1-rc.1"}`)
		default:
			t.Errorf("wrong feed %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	src := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "linux", "amd64", srv.Client().Transport)
	src.preferRC = true
	body, err := src.Manifest(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	for _, prefer := range []bool{true, false} {
		r, err := checkGitHubReleaseForTarget(t.Context(), srv.Client(), srv.URL, srv.URL, "org/app", "dev", releaseSelection{includeRC: true, preferRC: prefer}, "linux", "amd64")
		if err != nil || r == nil || isPrerelease(r.Version) != prefer {
			t.Fatalf("prefer RC=%t release=%+v err=%v", prefer, r, err)
		}
	}
}

func TestSystemDepsZeroGitHubAPICallsAcrossChannelsAndReadOnly(t *testing.T) {
	t.Parallel()

	var githubAPICalls atomic.Int32
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubAPICalls.Add(1)
		t.Errorf("unexpected api.github.com call: %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var webSrv *httptest.Server
	webSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/app/releases/latest":
			http.Redirect(w, r, webSrv.URL+"/org/app/releases/tag/v2.8.1", http.StatusFound)
		case "/org/app/releases/latest/download/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.1","notes":"- stable notes","date":"2026-12-27T05:45:02Z","url":%q}`, webSrv.URL+"/org/app/releases/download/v2.8.1/archive.tar.gz")
		case "/org/app/releases/download/v2.8.1/update-linux-amd64.json":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			fmt.Fprint(w, `{"version":"2.8.1","notes":"- .deb stable notes"}`)
		case "/org/app/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			fmt.Fprintf(w, `<feed><entry><updated>2026-12-29T05:00:00Z</updated><link rel="alternate" href="%s/org/app/releases/tag/v2.8.2-rc.2"/></entry><entry><updated>2026-12-27T05:45:02Z</updated><link rel="alternate" href="%s/org/app/releases/tag/v2.8.1"/></entry></feed>`, webSrv.URL, webSrv.URL)
		case "/org/app/releases/download/v2.8.2-rc.2/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.2-rc.2","notes":"- rc2 notes","date":"2026-12-29T05:00:00Z","url":%q}`, webSrv.URL+"/org/app/releases/download/v2.8.2-rc.2/archive.tar.gz")
		case "/org/app/releases/download/v2.8.2-rc.2/update-linux-amd64.json":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			fmt.Fprint(w, `{"version":"2.8.2-rc.2","notes":"- .deb rc2 notes"}`)
		case "/updates/desktop/main/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.2-rc.1.main.804.gbfc86fdd","notes":"- main notes","date":"2026-12-29T04:00:00Z","url":%q}`, webSrv.URL+"/updates/desktop/builds/bfc86fdd/archive.tar.gz")
		default:
			http.NotFound(w, r)
		}
	}))
	defer webSrv.Close()

	currentVer := "2.8.2-rc.1.main.795.g6342cbd9"
	fakeCheckSource := func(ctx context.Context, src mygo.UpdateSource, pre bool, accept func(string) (bool, error)) (*mygo.Update, error) {
		rc, err := src.Manifest(ctx, pre)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		var m struct {
			Version string `json:"version"`
			Notes   string `json:"notes"`
			Date    string `json:"date"`
		}
		if err := json.NewDecoder(rc).Decode(&m); err != nil {
			return nil, err
		}
		if accept != nil {
			ok, err := accept(m.Version)
			if err != nil || !ok {
				return nil, err
			}
		}
		dt, _ := time.Parse(time.RFC3339, m.Date)
		return &mygo.Update{Version: m.Version, Notes: m.Notes, Date: dt}, nil
	}

	deps := newSystemDeps(systemDepsConfig{
		transport:      webSrv.Client().Transport,
		mainFeedBase:   webSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     webSrv.URL,
		repo:           "org/app",
		goos:           "darwin",
		goarch:         "arm64",
		enabled:        func() bool { return true },
		currentVersion: func() string { return currentVer },
		setSource:      func(mygo.UpdateSource, bool) {},
		checkSource:    fakeCheckSource,
		relaunch:       func() {},
	})

	// Main check (795 -> 804) succeeds locally with 0 api.github.com calls.
	if r, err := deps.Check(t.Context(), ChannelMain); err != nil || r == nil || r.Version != "2.8.2-rc.1.main.804.gbfc86fdd" {
		t.Fatalf("Check(Main) = (%+v, %v)", r, err)
	}

	// Concurrent channel probes: Stable (2.8.1) is older, RC (2.8.2-rc.2) is newer.
	var wg sync.WaitGroup
	var stableErr, rcErr error
	var rcRel *Release
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, stableErr = deps.Probe(t.Context(), currentVer, ChannelStable)
	}()
	go func() {
		defer wg.Done()
		rcRel, rcErr = deps.Probe(t.Context(), currentVer, ChannelRC)
	}()
	wg.Wait()
	if !errors.Is(stableErr, ErrOlderChannel) {
		t.Fatalf("Probe(Stable) err = %v, want ErrOlderChannel", stableErr)
	}
	if rcErr != nil || rcRel == nil || rcRel.Version != "2.8.2-rc.2" {
		t.Fatalf("Probe(RC) = (%+v, %v), want 2.8.2-rc.2", rcRel, rcErr)
	}

	// Read-only (.deb) checks resolve Stable and RC via github.com web endpoints with 0 api.github.com calls.
	roDeps := newSystemDeps(systemDepsConfig{
		transport:      webSrv.Client().Transport,
		mainFeedBase:   webSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     webSrv.URL,
		repo:           "org/app",
		goos:           "linux",
		goarch:         "amd64",
		enabled:        func() bool { return false },
		currentVersion: func() string { return "2.8.0" },
		setSource:      func(mygo.UpdateSource, bool) {},
		relaunch:       func() {},
	})
	if r, err := roDeps.CheckFallback(t.Context(), "2.8.0", ChannelStable); err != nil || r == nil || r.Version != "2.8.1" || r.Notes == "" {
		t.Fatalf("read-only Stable = (%+v, %v)", r, err)
	}
	if r, err := roDeps.CheckFallback(t.Context(), "2.8.0", ChannelRC); err != nil || r == nil || r.Version != "2.8.2-rc.2" || r.Notes == "" {
		t.Fatalf("read-only RC = (%+v, %v)", r, err)
	}

	if githubAPICalls.Load() != 0 {
		t.Fatalf("expected 0 api.github.com calls, got %d", githubAPICalls.Load())
	}
}

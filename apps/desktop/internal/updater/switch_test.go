package updater

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestChannelSwitchUsesRunningCommit(t *testing.T) {
	t.Parallel()
	// The pending package and the online Main head may both be ahead of RC.
	// Neither participates in the comparison.
	for _, tc := range []struct {
		from, to                            Channel
		running, target, base, head, status string
		allow                               bool
	}{
		{ChannelMain, ChannelRC, "2.8.2-rc.1.main.789.g79b896c4", "2.8.1-rc.2", "79b896c4", "v2.8.1-rc.2", "ahead", true},
		{ChannelMain, ChannelStable, "2.8.2-main.106.g12345678", "2.8.1", "12345678", "v2.8.1", "identical", true},
		{ChannelStable, ChannelMain, "2.8.1", "2.8.2-main.106.g12345678", "v2.8.1", "12345678", "behind", false},
		{ChannelStable, ChannelRC, "2.8.1", "2.8.1-rc.2", "v2.8.1", "v2.8.1-rc.2", "identical", true},
		{ChannelRC, ChannelStable, "2.8.1-rc.2", "2.8.1", "v2.8.1-rc.2", "v2.8.1", "behind", false},
		{ChannelRC, ChannelMain, "2.8.1-rc.2", "2.8.2-main.106.g12345678", "v2.8.1-rc.2", "12345678", "ahead", true},
		{ChannelMain, ChannelRC, "2.8.2-rc.1.main.790.g55e90bde", "2.8.1-rc.2", "55e90bde", "v2.8.1-rc.2", "identical", true},
		{ChannelMain, ChannelRC, "2.8.2-main.106.g12345678", "2.8.2-rc.2", "12345678", "v2.8.2-rc.2", "diverged", false},
		{ChannelMain, ChannelStable, "2.8.2-main.106.g12345678", "2.8.2", "12345678", "v2.8.2", "offline", false},
	} {
		t.Run(string(tc.from)+"-"+string(tc.to)+"-"+tc.status, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/org/app/compare/"+tc.base+"..."+tc.head {
					t.Errorf("wrong comparison %s", r.URL.Path)
				}
				if tc.status == "offline" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprintf(w, `{"status":%q}`, tc.status)
			}))
			defer srv.Close()
			old, next := &testPrepared{}, &testPrepared{}
			var saved Channel
			h := newHarness(t, Deps{
				GOOS: "linux", GOARCH: "amd64", Enabled: func() bool { return true }, CurrentVersion: func() string { return tc.running },
				Probe: func(ctx context.Context, current string, ch Channel) (*Release, error) {
					if ch != tc.to {
						t.Errorf("probed %s", ch)
					}
					if err := compareBuilds(ctx, srv.Client(), srv.URL, "org/app", current, tc.target); err != nil {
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

func TestChannelRCSelectsLatestPublicationBeforeComparingCommits(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"v2.8.2-rc.1","published_at":"2026-12-27T15:49:13Z"},{"tag_name":"v2.8.1-rc.2","published_at":"2026-12-28T04:46:50Z"}]`)
	}))
	defer srv.Close()
	r, err := CheckGitHubReleaseForTarget(t.Context(), srv.Client(), srv.URL, "org/app", "dev", true, "linux", "amd64")
	if err != nil || r == nil || r.Version != "2.8.1-rc.2" {
		t.Fatalf("unexpected candidate: %+v %v", r, err)
	}
}

func TestChannelReleaseSearchPaginatesByPlatform(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"tag_name":"v2.8.2-rc.1","published_at":"2026-12-27T15:49:13Z"},{"tag_name":"v2.8.1-rc.2","published_at":"2026-12-28T04:46:50Z"}]`)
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
	if err != nil || r == nil || r.Version != "2.8.1-rc.2" {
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

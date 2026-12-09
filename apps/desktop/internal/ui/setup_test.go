package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
)

func setupApp(t *testing.T, s mode.Settings, show mode.Kind, opts ...func(*setup.Deps)) (*App, *fakeActions, *ui.Tester, *[][]string, func()) {
	t.Helper()
	var queue []func()
	post := func(fn func()) { queue = append(queue, fn) }
	drain := func() {
		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]
			fn()
		}
	}
	a, act := newTestApp(s)
	a.Setup, _ = fakeSetup(post, opts...)
	a.OpenSetup(show)
	tt := stillTester(a.View, 1280, 800)
	return a, act, tt, nil, drain
}

func TestNativeStandaloneSetupShowsAccountAndFolderOnly(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act, tt, _, _ := setupApp(t, mode.DefaultSettings(), mode.Standalone)
	if tt.HasText("Another machine") || tt.HasText("QEMU") || tt.HasText("Wrapper") {
		t.Fatalf("obsolete wrapper controls still shown: %q", tt.Texts())
	}
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("Start click: %v", err)
	}
	if act.applied == nil || act.applied.Mode != mode.Standalone {
		t.Fatalf("applied = %+v, want standalone", act.applied)
	}
	a.Settings.Mode = mode.Standalone
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: true, LoginSupported: true, Regions: []string{"us"}}
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "me@icloud.com", Region: "us", State: client.AccountActive}}
	a.Sync()
	tt.Frame()
	if !tt.HasText("Open AMDL") || !tt.HasText("me@icloud.com") {
		t.Fatalf("signed-in standalone setup missing Open AMDL or account: %q", tt.Texts())
	}
	if !tt.HasText("Connect to remote AMDL server") {
		t.Fatalf("standalone setup missing subtle remote link: %q", tt.Texts())
	}
}

func TestOpenSetupEmptyDefaultsToLocalWithRemoteFootnote(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _, tt, _, _ := setupApp(t, mode.DefaultSettings(), "")
	if a.su.mode != mode.Standalone {
		t.Fatalf("default setup mode = %q, want standalone", a.su.mode)
	}
	if err := tt.Click("Connect to remote AMDL server"); err != nil {
		t.Fatalf("click remote footnote: %v", err)
	}
	if a.su.mode != mode.Remote {
		t.Fatalf("after clicking remote footnote mode = %q, want remote", a.su.mode)
	}
}

func TestSetupRemoteWrapperCardToggle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, _, tt, _, _ := setupApp(t, s, mode.Standalone)
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: false, LoginSupported: true}
	a.Sync()
	tt.Frame()
	if !tt.HasText("Add decrypt-only remote wrapper") {
		t.Fatalf("credentials card missing remote wrapper toggle: %q", tt.Texts())
	}
	if err := tt.Click("Add decrypt-only remote wrapper"); err != nil {
		t.Fatalf("click remote wrapper toggle: %v", err)
	}
	tt.Frame()
	if !a.su.remoteWrapperMode || !tt.HasText("Connect Remote Wrapper") || !tt.HasText("Sign in with Apple ID instead") {
		t.Fatalf("remote wrapper card not shown: mode=%v texts=%q", a.su.remoteWrapperMode, tt.Texts())
	}
	if err := tt.Click("Sign in with Apple ID instead"); err != nil {
		t.Fatalf("click back to Apple ID: %v", err)
	}
	tt.Frame()
	if a.su.remoteWrapperMode {
		t.Fatalf("expected remoteWrapperMode=false after back click")
	}
}

func TestFirstLaunchSetupShowsSignInImmediatelyWhileStarting(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(mode.DefaultSettings())
	a.OpenSetup("")
	a.Settings.Mode = mode.Standalone
	act.starting = true
	tt := stillTester(a.View, 1280, 800)

	if !a.su.first {
		t.Fatalf("expected first=true on initial empty mode")
	}
	if tt.HasText("Start") {
		t.Fatalf("first launch should not show Start button: %q", tt.Texts())
	}
	if !tt.HasText("Apple ID") || !tt.HasText("Password") || !tt.HasText("Log in") {
		t.Fatalf("first launch missing direct sign-in inputs while starting: %q", tt.Texts())
	}

	// Startup failure still surfaces immediately with Restart.
	act.starting = false
	act.startErr = "port locked"
	a.Sync()
	tt.Frame()
	if !tt.HasText("port locked") || !tt.HasText("Restart") {
		t.Fatalf("start error not shown: %q", tt.Texts())
	}

	// Existing signed-in local backend flips cleanly to Ready.
	act.startErr = ""
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: true, LoginSupported: true, Regions: []string{"us"}}
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "me@icloud.com", Region: "us", State: client.AccountActive}}
	a.Sync()
	tt.Frame()
	if !tt.HasText("Open AMDL") || !tt.HasText("me@icloud.com") {
		t.Fatalf("expected signed-in ready state, got: %q", tt.Texts())
	}
}

func TestSetupLocalPollsImmediatelyOnClientConnect(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/wrapper/status":
			_, _ = w.Write([]byte(`{"ready":true,"logged_in":false,"regions":[],"login_supported":true}`))
		case "/api/v1/accounts":
			_, _ = w.Write([]byte(`{"accounts":[]}`))
		case "/api/v1/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/system":
			_, _ = w.Write([]byte(`{"version":"2.3.0","jobs":{}}`))
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	posted := make(chan func(), 64)
	post := func(fn func()) { posted <- fn }
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	act := &fakeActions{}
	su, _ := fakeSetup(post)
	a := &App{Store: store.New(post, nil), Art: artwork.New(post), Settings: s, Act: act, Theme: "dark", Setup: su, FlatBackdrop: true}
	defer a.Store.Close()
	a.OpenSetup(mode.Standalone)
	tt := stillTester(a.View, 1280, 800)

	// Render once while Store.Client() is nil (embedded backend still starting).
	if a.Store.Server.Wrapper != nil {
		t.Fatalf("expected nil Wrapper before connect")
	}

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a.Store.Connect(cl)
	a.Sync()
	tt.Frame()

	// Expect WatchServerWithin to fire right away on client attach without waiting serverEvery (2s).
	deadline := time.After(500 * time.Millisecond)
	for a.Store.Server.Wrapper == nil || !a.Store.Server.Wrapper.Ready {
		select {
		case fn := <-posted:
			fn()
			a.Sync()
			tt.Frame()
		case <-deadline:
			t.Fatalf("setupLocal did not poll server immediately after Connect (wrapper=%+v)", a.Store.Server.Wrapper)
		}
	}
	if !tt.HasText("Apple ID") || !tt.HasText("Password") {
		t.Fatalf("sign-in form did not appear immediately after ready: %q", tt.Texts())
	}
}

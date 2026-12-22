package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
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
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "me@icloud.com", Region: "us", Enabled: true, State: client.AccountActive}}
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
	if slices.Contains(tt.Texts(), "Start") {
		t.Fatalf("first launch should not show Start button: %q", tt.Texts())
	}
	if !tt.HasText("Starting AMDL") {
		t.Fatalf("first launch missing inline Starting AMDL status while starting: %q", tt.Texts())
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
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "me@icloud.com", Region: "us", Enabled: true, State: client.AccountActive}}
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

	th := testkit.NewThread(t)
	post := th.Post
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	act := &fakeActions{}
	su, _ := fakeSetup(post)
	a := &App{Store: store.New(post, nil), Art: artwork.New(post), Settings: s, Act: act, Theme: "dark", Setup: su, FlatBackdrop: true}
	defer a.Store.Close()
	a.OpenSetup(mode.Standalone)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	// Render once while Store.Client() is nil (embedded backend still starting).
	if a.Store.Server.Wrapper != nil {
		t.Fatalf("expected nil Wrapper before connect")
	}

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	// Keep the virtual clock before the first periodic poll. A slow
	// HTTP response must not be confused with a delayed request.
	connected := a.uiCtx().Now()
	a.Store.Connect(cl)
	a.Sync()
	tt.Frame()
	th.Until(func() bool { return a.Store.Server.Wrapper != nil && a.Store.Server.Wrapper.Ready })
	if elapsed := a.uiCtx().Now().Sub(connected); elapsed >= serverEvery {
		t.Fatalf("setup waited until the periodic poll: %s", elapsed)
	}
	a.Sync()
	tt.Frame()
	if !tt.HasText("Apple ID") || !tt.HasText("Password") {
		t.Fatalf("sign-in form did not appear immediately after ready: %q", tt.Texts())
	}
}

func TestSetupSignInFooterSingleRowAndHeightSpring(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	a, _ := newTestApp(s)
	a.OpenSetup("")
	a.Settings.Mode = mode.Standalone
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: false, LoginSupported: true}

	tt := ui.NewTester(a.View, 820, 620)
	defer tt.Close()
	const step = time.Second / 60
	for range 4 {
		tt.Advance(step)
		tt.Frame()
	}

	footerY := func(middle string) float32 {
		t.Helper()
		first, ok := tt.Find("Finish later")
		if !ok || first.H <= 0 {
			t.Fatal("missing Finish later in footer")
		}
		y := first.Center().Y
		for _, label := range []string{middle, "Connect to remote AMDL server"} {
			r, ok := tt.Find(label)
			if !ok || r.H <= 0 || abs32(r.Center().Y-y) > 1 {
				t.Fatalf("footer link %q at %v, want same row as %v", label, r, first)
			}
		}
		return y
	}
	footerY("Add decrypt-only remote wrapper")

	// Switch to Remote Wrapper: Back link moves into the same footer row.
	if err := tt.Click("Add decrypt-only remote wrapper"); err != nil {
		t.Fatalf("click remote wrapper link: %v", err)
	}
	for range 24 {
		tt.Advance(step)
		tt.Frame()
	}
	const back = "Sign in with Apple ID instead"
	footerY(back)

	// Successful probe shows latency inside the Test button without expanding an error row.
	a.su.rwAddr = "https://wrapper.example.com"
	a.su.rwAddrSig.Set("https://wrapper.example.com")
	a.Store.Config.Probes = map[string]store.NetworkProbe{
		setupRemoteWrapperProbeKey: {
			Value:     "https://wrapper.example.com",
			Done:      true,
			Succeeded: true,
			LatencyMS: 38,
			Detail:    "us, jp",
		},
	}
	a.Sync()
	tt.Frame()
	if !tt.HasText("38 ms") {
		t.Fatalf("probe latency not rendered inside Test button: %q", tt.Texts())
	}
	for range 24 {
		tt.Advance(step)
		tt.Frame()
	}

	before := footerY(back)
	// Failed probe tints Test button red and expands the error line below Connect via spring.
	a.Store.Config.Probes[setupRemoteWrapperProbeKey] = store.NetworkProbe{
		Value:     "https://wrapper.example.com",
		Done:      true,
		Succeeded: false,
		Err:       "dial tcp: connection refused",
	}
	a.Sync()
	tt.Frame()
	if !tt.HasText("Failed") || !tt.HasText("dial tcp: connection refused") {
		t.Fatalf("probe failure not rendered on button and bottom slot: %q", tt.Texts())
	}
	tt.Frame()
	tt.Frame()
	mid := footerY(back)
	for range 24 {
		tt.Advance(step)
		tt.Frame()
	}

	if end := footerY(back); mid <= before || mid >= end {
		t.Fatalf("footer did not animate down for the error: %.2f -> %.2f -> %.2f", before, mid, end)
	}

	// Returning via footer link restores Apple ID sign-in cleanly.
	if err := tt.Click("Sign in with Apple ID instead"); err != nil {
		t.Fatalf("click back to Apple ID in footer: %v", err)
	}
	for range 24 {
		tt.Advance(step)
		tt.Frame()
	}
	if a.su.remoteWrapperMode || !tt.HasText("Add decrypt-only remote wrapper") {
		t.Fatalf("expected return to Apple ID sign-in, mode=%v texts=%q", a.su.remoteWrapperMode, tt.Texts())
	}
}

func TestSetupUpgradeScreenClearTransitionsToPrefilledSignIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, act := newTestApp(s)
	legacy := &mode.LegacyWrapper{
		WrapperAddress:  "http://127.0.0.1:10020",
		HasWrapperToken: true,
		HasWrapperDir:   true,
		Accounts: []mode.LegacyAccount{
			{ID: "legacy-1", Name: "me@icloud.com", Region: "cn"},
			{ID: "legacy-2", Name: "us@icloud.com", Region: "us"},
		},
		PrefillEmail: "me@icloud.com",
	}

	var finishClear func(string)
	act.clearLegacyFn = func(done func(string)) {
		finishClear = done
	}

	a.OpenUpgrade(legacy)
	tt := stillTester(a.View, 1280, 800)

	// Step 1: architecture overview + what stays intact.
	for _, want := range []string{
		"Welcome to the new AMDL",
		"Music, history & settings stay intact",
		"Continue",
		"Keep current config",
	} {
		if !tt.HasText(want) {
			t.Fatalf("upgrade step 1 missing %q in %q", want, tt.Texts())
		}
	}
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("click Continue: %v", err)
	}
	tt.Frame()

	// Step 2: detected legacy items + confirm cleanup.
	for _, want := range []string{
		"Confirm legacy items to clear",
		"http://127.0.0.1:10020",
		"me@icloud.com and 1 more",
		"Back",
		"Clear legacy config and continue",
		"Keep current config",
	} {
		if !tt.HasText(want) {
			t.Fatalf("upgrade step 2 missing %q in %q", want, tt.Texts())
		}
	}

	// Clicking clear transitions to busy state; error keeps the screen open.
	if err := tt.Click("Clear legacy config and continue"); err != nil {
		t.Fatalf("click clear: %v", err)
	}
	tt.Frame()
	if act.legacyClearCalls != 1 || !tt.HasText("Clearing…") {
		t.Fatalf("expected busy clearing state, calls=%d texts=%q", act.legacyClearCalls, tt.Texts())
	}
	finishClear("permission denied")
	tt.Frame()
	if !tt.HasText("permission denied") || a.su.upgrade == nil {
		t.Fatalf("expected inline error on failed clear: upgrade=%v texts=%q", a.su.upgrade, tt.Texts())
	}

	// Retrying succeeds and glides directly into Apple ID sign-in with email prefilled.
	if err := tt.Click("Clear legacy config and continue"); err != nil {
		t.Fatalf("retry click clear: %v", err)
	}
	tt.Frame()
	act.starting = true
	finishClear("")
	tt.Frame()
	if a.su.upgrade != nil || a.Screen != ScreenSetup {
		t.Fatalf("expected native sign-in on setup screen, upgrade=%v screen=%v", a.su.upgrade, a.Screen)
	}
	if a.su.login.user != "me@icloud.com" || a.su.login.userSig.Peek() != "me@icloud.com" {
		t.Fatalf("expected prefilled email me@icloud.com, got user=%q sig=%q", a.su.login.user, a.su.login.userSig.Peek())
	}
	if !tt.HasText("Sign in to Apple Music") || !tt.HasText("Log in") {
		t.Fatalf("sign-in card missing after upgrade clear: %q", tt.Texts())
	}
}

func TestSetupUpgradeScreenKeepConfigSkipsToHome(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, act := newTestApp(s)
	a.OpenUpgrade(&mode.LegacyWrapper{
		WrapperAddress: "http://127.0.0.1:10020",
	})
	tt := stillTester(a.View, 1280, 800)

	if err := tt.Click("Keep current config"); err != nil {
		t.Fatalf("click keep: %v", err)
	}
	tt.Frame()
	if act.legacySkipCalls != 1 || a.su.upgrade != nil || a.Screen != ScreenHome {
		t.Fatalf("keep did not dismiss to home: skips=%d upgrade=%v screen=%v", act.legacySkipCalls, a.su.upgrade, a.Screen)
	}
}

func TestSetupInlineStartupStatusAndQueuedLogin(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var loginCalls atomic.Int32
	var gotUser, gotPass atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/wrapper/login":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotUser.Store(body["username"])
			gotPass.Store(body["password"])
			loginCalls.Add(1)
			_, _ = w.Write([]byte(`{"status":"2fa_required","login_id":"login-1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	act := &fakeActions{starting: true}
	a := &App{Store: store.New(th.Post, nil), Art: artwork.New(th.Post), Settings: s, Act: act, Theme: "dark", FlatBackdrop: true}
	defer a.Store.Close()
	a.OpenSetup("")
	a.Settings.Mode = mode.Standalone
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	// Inline startup status strip appears while starting on both Apple ID and remote wrapper faces.
	if !tt.HasText("Starting AMDL") {
		t.Fatalf("expected inline Starting AMDL indicator on sign-in card: %q", tt.Texts())
	}
	if err := tt.Click("Add decrypt-only remote wrapper"); err != nil {
		t.Fatalf("switch to remote wrapper: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Starting AMDL") {
		t.Fatalf("expected inline Starting AMDL indicator on remote wrapper card: %q", tt.Texts())
	}
	if err := tt.Click("Sign in with Apple ID instead"); err != nil {
		t.Fatalf("switch back to Apple ID: %v", err)
	}
	tt.Frame()

	// Type credentials while backend is still starting and click Log in -> queued state with Cancel.
	if err := tt.Click("Apple ID"); err != nil {
		t.Fatalf("focus Apple ID: %v", err)
	}
	tt.Type("me@icloud.com")
	if err := tt.Click("Password"); err != nil {
		t.Fatalf("focus Password: %v", err)
	}
	tt.Type("secret-pass")
	tt.Frame()

	if err := tt.Click("Log in"); err != nil {
		t.Fatalf("click Log in while starting: %v", err)
	}
	tt.Frame()
	if a.su.pendingSubmit != setupPendingLogin {
		t.Fatalf("pendingSubmit = %v, want setupPendingLogin", a.su.pendingSubmit)
	}
	if !tt.HasText("Starting…") || !tt.HasText("Cancel") {
		t.Fatalf("expected queued waiting state with Cancel: %q", tt.Texts())
	}

	// Clicking Cancel clears the queued submission.
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	if a.su.pendingSubmit != setupPendingNone || !tt.HasText("Log in") {
		t.Fatalf("Cancel did not clear pending submit: pending=%v texts=%q", a.su.pendingSubmit, tt.Texts())
	}

	// Pressing Enter queues again; editing credentials clears the queue.
	if err := tt.Click("Password"); err != nil {
		t.Fatalf("focus Password for Enter: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.su.pendingSubmit != setupPendingLogin {
		t.Fatalf("Enter did not queue login: pending=%v", a.su.pendingSubmit)
	}
	tt.Type("2")
	tt.Frame()
	if a.su.pendingSubmit != setupPendingNone {
		t.Fatalf("editing Password did not clear pending login: pending=%v", a.su.pendingSubmit)
	}

	// Queue again via Enter, then become ready -> StartLogin fires automatically.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.su.pendingSubmit != setupPendingLogin {
		t.Fatalf("second Enter did not queue login: pending=%v", a.su.pendingSubmit)
	}

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a.Store.Connect(cl)
	act.starting = false
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: false, LoginSupported: true}
	a.Sync()
	if a.su.pendingSubmit != setupPendingLogin {
		t.Fatalf("flushPendingSetupSubmit ran re-entrantly inside WatchFunc: pending=%v", a.su.pendingSubmit)
	}
	// Second Sync before the posted flush runs must not double-schedule StartLogin.
	a.Sync()
	tt.Frame()

	th.Until(func() bool { return loginCalls.Load() == 1 })
	if loginCalls.Load() != 1 {
		t.Fatalf("loginCalls = %d, want 1", loginCalls.Load())
	}
	if gotUser.Load() != "me@icloud.com" || gotPass.Load() != "secret-pass2" {
		t.Fatalf("queued login sent (%v, %v), want (me@icloud.com, secret-pass2)", gotUser.Load(), gotPass.Load())
	}
	if tt.HasText("Starting AMDL") {
		t.Fatalf("inline Starting AMDL strip should hide once ready: %q", tt.Texts())
	}
}

func TestSetupQueuedRemoteWrapperConnectAndClearing(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var configPuts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/config" && r.Method == http.MethodPut {
			configPuts.Add(1)
			_, _ = w.Write([]byte(`{"wrapper":{"address":"https://rw.example.com","enabled":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	act := &fakeActions{starting: true}
	a := &App{Store: store.New(th.Post, nil), Art: artwork.New(th.Post), Settings: s, Act: act, Theme: "dark", FlatBackdrop: true}
	defer a.Store.Close()
	a.OpenSetup("")
	a.Settings.Mode = mode.Standalone
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	if err := tt.Click("Add decrypt-only remote wrapper"); err != nil {
		t.Fatalf("switch to remote wrapper: %v", err)
	}
	tt.Frame()

	if err := tt.Click("https://wrapper.example.com"); err != nil {
		t.Fatalf("focus wrapper URL: %v", err)
	}
	tt.Type("https://rw.example.com")
	tt.Frame()

	// Queue via Connect button, then switch to Apple ID -> pending submit must clear.
	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("click Connect while starting: %v", err)
	}
	tt.Frame()
	if a.su.pendingSubmit != setupPendingRemoteWrapper || !tt.HasText("Starting…") || !tt.HasText("Cancel") {
		t.Fatalf("expected queued remote wrapper state: pending=%v texts=%q", a.su.pendingSubmit, tt.Texts())
	}
	if err := tt.Click("Sign in with Apple ID instead"); err != nil {
		t.Fatalf("switch back to Apple ID: %v", err)
	}
	tt.Frame()
	if a.su.pendingSubmit != setupPendingNone {
		t.Fatalf("mode switch did not clear pending remote wrapper: %v", a.su.pendingSubmit)
	}

	// Switch back, queue via Enter, hit startup error -> pending submit must clear.
	if err := tt.Click("Add decrypt-only remote wrapper"); err != nil {
		t.Fatalf("switch to remote wrapper again: %v", err)
	}
	tt.Frame()
	if err := tt.Click("https://wrapper.example.com"); err != nil {
		t.Fatalf("focus wrapper URL again: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.su.pendingSubmit != setupPendingRemoteWrapper {
		t.Fatalf("Enter did not queue remote wrapper: %v", a.su.pendingSubmit)
	}
	act.starting = false
	act.startErr = "backend exited"
	a.Sync()
	tt.Frame()
	if a.su.pendingSubmit != setupPendingNone {
		t.Fatalf("startup error did not clear pending remote wrapper: %v", a.su.pendingSubmit)
	}

	// Recover to starting, queue again, then become ready -> SetRemoteWrapper fires automatically.
	act.startErr = ""
	act.starting = true
	a.Sync()
	tt.Frame()
	if err := tt.Click("Connect"); err != nil {
		t.Fatalf("click Connect after restart: %v", err)
	}
	tt.Frame()
	if a.su.pendingSubmit != setupPendingRemoteWrapper {
		t.Fatalf("Connect did not queue remote wrapper: %v", a.su.pendingSubmit)
	}

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a.Store.Connect(cl)
	act.starting = false
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: false, LoginSupported: true}
	a.Sync()
	tt.Frame()

	th.Until(func() bool { return configPuts.Load() == 1 })
}

func TestSetupStartErrHeroWrapsLongErrorAndCopiesClipboard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	a, act := newTestApp(s)
	a.OpenSetup("")
	a.Settings.Mode = mode.Standalone
	longErr := strings.Repeat("listen tcp 127.0.0.1:18080: address already in use — ", 4) + "check running processes"
	act.starting = false
	act.startErr = longErr

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	// Dedicated startup error hero copy replaces sign-in copy.
	if !tt.HasText(locales.SetupStartErrTitle()) || !tt.HasText(locales.SetupStartErrSubtitle()) {
		t.Fatalf("missing startup error hero copy: %q", tt.Texts())
	}
	if tt.HasText(locales.SetupSignInTitle()) || tt.HasText(locales.SetupSignInSubtitle()) {
		t.Fatalf("startup error screen must not keep sign-in hero copy: %q", tt.Texts())
	}

	// Long error text wraps across multiple lines without single-line clipping.
	r, ok := tt.Find(longErr)
	if !ok {
		t.Fatalf("long startup error text not rendered: %q", tt.Texts())
	}
	if r.H < 30 {
		t.Fatalf("expected multi-line wrapped startup error (h >= 30), got h=%.1f w=%.1f", r.H, r.W)
	}

	// Copy button copies full StartErr to clipboard and shows Copied feedback.
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tt.Frame()
	if tt.Clipboard() != longErr {
		t.Fatalf("clipboard = %q, want %q", tt.Clipboard(), longErr)
	}
	if !tt.HasText("Copied") {
		t.Fatalf("expected Copied feedback after Copy click: %q", tt.Texts())
	}
}

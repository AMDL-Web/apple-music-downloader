package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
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
	if !tt.HasText("Connect to a LAN or remote server…") {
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
	if err := tt.Click("Connect to a LAN or remote server…"); err != nil {
		t.Fatalf("click remote footnote: %v", err)
	}
	if a.su.mode != mode.Remote {
		t.Fatalf("after clicking remote footnote mode = %q, want remote", a.su.mode)
	}
}

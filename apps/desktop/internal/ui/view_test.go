package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/fontpack"
)

type fakeActions struct {
	applied    *mode.Settings
	reconnects int
	startErr   string
	// copied is the last text put on the clipboard.
	copied string
	// revealed is the last path handed to Reveal.
	revealed string
	// exportDiagFn overrides ExportDiagnostics when set.
	exportDiagFn    func(done func(string, string))
	exportRuleFn    func(string, string, func(bool, error))
	exportConfigFn  func(done func(string, string))
	importConfigFn  func(done func(client.ConfigImportResult, bool, string))
	localCreds      bool
	exportCredsFn   func(selector, defaultName string, done func(string, string))
	importCredsFn   func(done func(AccountImportResult))
	importWrapperFn func(done func(AccountImportResult))
	resetLockedFn   func(selector string, done func(string))
	// clipboard is what ClipboardText returns.
	clipboard string
	// shown counts ShowWindow calls; onShow runs when ShowWindow is called.
	shown  int
	onShow func()
	// openedURL is the last URL handed to OpenURL.
	openedURL string
	// starting is Starting's answer: the app's own backend starts.
	starting bool
	// chosenLocale records the locale passed to SetLocale.
	chosenLocale string
	// legacyClearCalls and legacySkipCalls record v2.4 upgrade guide actions.
	legacyClearCalls int
	legacySkipCalls  int
	clearLegacyFn    func(done func(string))
	// cliStatus and optional hooks simulate desktop CLI PATH installation.
	cliStatus    cliinstall.Status
	installCLIFn func(force bool, done func(cliinstall.Status, string))
	uninstCLIFn  func(done func(cliinstall.Status, string))
	// shareExtStatus and hooks simulate the bundled macOS Share Extension.
	shareExtStatus        shareext.Status
	setShareExtFn         func(enabled bool, done func(shareext.Status, string))
	openShareExtSettingsN int
	// fontPackStatus and hooks simulate on-demand IBM Plex Sans SC/JP pack.
	fontPackStatus   fontpack.Status
	plexReady        bool
	installFontCalls int
	uninstFontCalls  int
	installFontFn    func()
	uninstFontFn     func()
	redeemTicketFn   func(server, ticket string, done func(WrapperRedeemResult))
}

func (f *fakeActions) ApplySettings(s mode.Settings)         { f.applied = &s }
func (f *fakeActions) TestServer(string, func([]mode.Check)) {}
func (f *fakeActions) Reveal(p string)                       { f.revealed = p }
func (f *fakeActions) CopyText(s string)                     { f.copied = s }
func (f *fakeActions) ClipboardText() string                 { return f.clipboard }
func (f *fakeActions) ChooseFolder(string, func(string))     {}
func (f *fakeActions) ExportRuleJSON(name, data string, done func(bool, error)) {
	if f.exportRuleFn != nil {
		f.exportRuleFn(name, data, done)
	}
}

func (f *fakeActions) ExportDiagnostics(done func(string, string)) {
	if f.exportDiagFn != nil {
		f.exportDiagFn(done)
	}
}

func (f *fakeActions) ExportPortableConfig(done func(string, string)) {
	if f.exportConfigFn != nil {
		f.exportConfigFn(done)
	}
}

func (f *fakeActions) ImportPortableConfig(done func(client.ConfigImportResult, bool, string)) {
	if f.importConfigFn != nil {
		f.importConfigFn(done)
	}
}

func (f *fakeActions) CanManageLocalCredentials() bool { return f.localCreds }

func (f *fakeActions) ExportAccountBundle(selector, defaultName string, done func(string, string)) {
	if f.exportCredsFn != nil {
		f.exportCredsFn(selector, defaultName, done)
	}
}

func (f *fakeActions) ImportAccountBundle(done func(AccountImportResult)) {
	if f.importCredsFn != nil {
		f.importCredsFn(done)
	}
}

func (f *fakeActions) ImportWrapperDir(done func(AccountImportResult)) {
	if f.importWrapperFn != nil {
		f.importWrapperFn(done)
	}
}

func (f *fakeActions) ResetLockedAccount(selector string, done func(string)) {
	if f.resetLockedFn != nil {
		f.resetLockedFn(selector, done)
	}
}
func (f *fakeActions) ShowWindow() {
	f.shown++
	if f.onShow != nil {
		f.onShow()
	}
}
func (f *fakeActions) FitPanel(float32)                {}
func (f *fakeActions) Starting() bool                  { return f.starting }
func (f *fakeActions) StartErr() string                { return f.startErr }
func (f *fakeActions) Shared() string                  { return "" }
func (f *fakeActions) Reconnect()                      { f.reconnects++ }
func (f *fakeActions) ChooseFile(string, func(string)) {}
func (f *fakeActions) OpenURL(u string)                { f.openedURL = u }
func (f *fakeActions) ChosenLocale() string            { return f.chosenLocale }
func (f *fakeActions) SetLocale(tag string)            { f.chosenLocale = tag }
func (f *fakeActions) ClearLegacyWrapper(done func(string)) {
	f.legacyClearCalls++
	if f.clearLegacyFn != nil {
		f.clearLegacyFn(done)
		return
	}
	if done != nil {
		done("")
	}
}
func (f *fakeActions) RedeemWrapperTicket(server, ticket string, done func(WrapperRedeemResult)) {
	if f.redeemTicketFn != nil {
		f.redeemTicketFn(server, ticket, done)
		return
	}
	if done != nil {
		done(WrapperRedeemResult{Err: "not configured"})
	}
}
func (f *fakeActions) SkipLegacyWrapper() { f.legacySkipCalls++ }
func (f *fakeActions) CLIStatus() cliinstall.Status {
	if f.cliStatus.State == cliinstall.StateUnavailable && f.cliStatus.Reason == "" && f.cliStatus.TargetPath == "" {
		return cliinstall.Status{State: cliinstall.StateNotInstalled, TargetPath: "/usr/local/bin/amdl"}
	}
	return f.cliStatus
}
func (f *fakeActions) InstallCLI(force bool, done func(cliinstall.Status, string)) {
	if f.installCLIFn != nil {
		f.installCLIFn(force, done)
		return
	}
	f.cliStatus.State = cliinstall.StateInstalled
	if f.cliStatus.TargetPath == "" {
		f.cliStatus.TargetPath = "/usr/local/bin/amdl"
	}
	f.cliStatus.ActivePath = f.cliStatus.TargetPath
	if done != nil {
		done(f.cliStatus, "")
	}
}
func (f *fakeActions) UninstallCLI(done func(cliinstall.Status, string)) {
	if f.uninstCLIFn != nil {
		f.uninstCLIFn(done)
		return
	}
	f.cliStatus.State = cliinstall.StateNotInstalled
	f.cliStatus.ActivePath = ""
	if done != nil {
		done(f.cliStatus, "")
	}
}
func (f *fakeActions) ShareExtensionStatus() shareext.Status { return f.shareExtStatus }
func (f *fakeActions) SetShareExtensionEnabled(enabled bool, done func(shareext.Status, string)) {
	if f.setShareExtFn != nil {
		f.setShareExtFn(enabled, done)
		return
	}
	if enabled {
		f.shareExtStatus.State = shareext.StateEnabled
	} else {
		f.shareExtStatus.State = shareext.StateDisabled
	}
	if done != nil {
		done(f.shareExtStatus, "")
	}
}
func (f *fakeActions) OpenShareExtensionSettings() { f.openShareExtSettingsN++ }
func (f *fakeActions) FontPackStatus() fontpack.Status {
	if f.fontPackStatus.State == "" {
		return fontpack.Status{State: fontpack.StateUnavailable}
	}
	return f.fontPackStatus
}
func (f *fakeActions) InstallFontPack() {
	f.installFontCalls++
	if f.installFontFn != nil {
		f.installFontFn()
	}
}
func (f *fakeActions) UninstallFontPack() {
	f.uninstFontCalls++
	if f.uninstFontFn != nil {
		f.uninstFontFn()
	}
}
func (f *fakeActions) PlexFontsReady() bool {
	return f.plexReady
}

// stillTester is a Tester of view in a w×h window whose desktop asks for
// less motion from the first frame on. A Tester renders each frame in
// software, and a running stage bar's stripes ask for frames until 20 of
// them ran; still, every input's frames settle at once, which keeps the
// race detector's run of this package short.
func stillTester(view func(), w, h float32) *ui.Tester {
	return ui.NewTesterWith(view, w, h, ui.TesterOptions{ReduceMotion: true, Preferences: ui.Preferences{ReduceMotion: true}})
}

func newTestApp(s mode.Settings) (*App, *fakeActions) {
	var a *App
	post := func(fn func()) {
		fn()
		if a != nil {
			a.Sync()
		}
	}
	act := &fakeActions{}
	su, _ := fakeSetup(post)
	// The backdrop's light is drawn only by the tests that look at it.
	a = &App{Store: store.New(post, nil), Art: artwork.New(post), Settings: s, Act: act, Theme: "dark", Setup: su, FlatBackdrop: true}
	return a, act
}

func TestQueueWaitsForTheFirstList(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	a.Screen = ScreenQueue
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	if !tt.HasText("Connecting…") || !tt.HasText("nas:18570") {
		t.Fatalf("texts %q", tt.Texts())
	}
	// A window too narrow for the sidebar closes it.
	tt.Resize(820, 560)
	tt.Advance(sidebarSlide)
	tt.Frame()
	if tt.HasText("nas:18570") {
		t.Error("the narrow window still shows the sidebar's connection card")
	}
	if !tt.HasExactText("Connecting…") || tt.HasExactText("Tidal Rooms") {
		t.Fatalf("queue did not wait for the first list: %q", tt.Texts())
	}
	// Deliver the first feed and lists to the same mounted window.
	run(func() bool { return a.Store.Loaded })
	tt.Frame()
	if tt.HasText("Connecting…") || !tt.HasExactText("Tidal Rooms") {
		t.Errorf("the first list did not replace the placeholder: %q", tt.Texts())
	}
}

func TestSidebarFollowsTheUserThenTheWidth(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	tt := ui.NewTester(a.View, 1280, 800)
	if !a.SidebarShown() {
		t.Fatal("a wide window opens with the sidebar closed")
	}
	if err := tt.Click("Hide the sidebar"); err != nil {
		t.Fatal(err)
	}
	if a.SidebarShown() || act.applied == nil || !act.applied.HideSidebar {
		t.Fatalf("after hiding: shown %v, saved %+v", a.SidebarShown(), act.applied)
	}
	tt.Advance(sidebarSlide)
	tt.Frame()
	if err := tt.Click("Show the sidebar"); err != nil {
		t.Fatal(err)
	}
	if !a.SidebarShown() || act.applied.HideSidebar {
		t.Fatalf("after showing: shown %v, saved %+v", a.SidebarShown(), act.applied)
	}
	// Check the boundary before the user overrides the narrow layout.
	tt.Resize(sidebarFits, 800)
	tt.Frame()
	if !a.SidebarShown() {
		t.Fatalf("sidebar closed at its minimum fitting width of %d DIP", sidebarFits)
	}
	tt.Resize(sidebarFits-1, 800)
	tt.Frame()
	if a.SidebarShown() {
		t.Fatalf("sidebar stayed open one DIP below %d", sidebarFits)
	}
	// Narrowed, the window closes it; opened there, it stays until the
	// window is wide again, which keeps the user's choice.
	tt.Resize(820, 560)
	tt.Frame()
	if a.SidebarShown() {
		t.Fatal("the narrow window kept the sidebar")
	}
	a.ToggleSidebar()
	tt.Frame()
	if !a.SidebarShown() || act.applied.HideSidebar {
		t.Fatalf("opened in the narrow window: shown %v, saved %+v", a.SidebarShown(), act.applied)
	}
	tt.Resize(1280, 800)
	tt.Frame()
	tt.Resize(820, 560)
	tt.Frame()
	if a.SidebarShown() {
		t.Error("narrowed again, the window kept the sidebar the user opened in the last narrow spell")
	}
}

func fakeSetup(post func(func()), opts ...func(*setup.Deps)) (*setup.Setup, *[][]string) {
	var ran [][]string
	deps := setup.Deps{}
	for _, o := range opts {
		o(&deps)
	}
	return setup.New(post, deps), &ran
}

// Where the window shows its material, the sidebar shows it: nothing in
// the view, the root included, paints over it, while the content stays
// opaque. Reduce Transparency (Opaque) gives the sidebar its own ground.
func TestSidebarShowsTheMaterial(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{Mode: mode.Remote, RemoteURL: "http://nas:18570"})
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetVibrancy(true)
	tt.Frame()
	img := testImage(t, tt)
	b := img.Bounds()
	side := img.RGBAAt(b.Dx()*100/1280, b.Dy()*700/800)
	page := img.RGBAAt(b.Dx()*900/1280, b.Dy()*700/800)
	if side.A != 0 {
		t.Errorf("the sidebar covers the material: %v", side)
	}
	if page.A != 255 {
		t.Errorf("the content shows the material: %v", page)
	}
	a.SetOpaque(true)
	tt.Frame()
	if side := testImage(t, tt).RGBAAt(b.Dx()*100/1280, b.Dy()*700/800); side.A != 255 {
		t.Errorf("with Reduce Transparency the sidebar is not opaque: %v", side)
	}
}

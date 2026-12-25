package app

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/fontpack"
)

// The setup screen's shots: staged states rendered offscreen in both themes.

type shotActions struct {
	starting bool
	startErr string
}

func (shotActions) ApplySettings(mode.Settings)                      {}
func (shotActions) TestServer(string, func([]mode.Check))            {}
func (shotActions) Reveal(string)                                    {}
func (shotActions) CopyText(string)                                  {}
func (shotActions) ClipboardText() string                            { return "" }
func (shotActions) ChooseFolder(string, func(string))                {}
func (shotActions) ExportRuleJSON(string, string, func(bool, error)) {}

func (shotActions) ExportDiagnostics(func(string, string))                              {}
func (shotActions) ExportPortableConfig(func(string, string))                           {}
func (shotActions) ImportPortableConfig(func(client.ConfigImportResult, bool, string))  {}
func (shotActions) CanManageLocalCredentials() bool                                     { return false }
func (shotActions) ExportAccountBundle(string, string, func(string, string))            {}
func (shotActions) ImportAccountBundle(func(appui.AccountImportResult))                 {}
func (shotActions) ImportWrapperDir(func(appui.AccountImportResult))                    {}
func (shotActions) ResetLockedAccount(string, func(string))                             {}
func (shotActions) ShowWindow()                                                         {}
func (shotActions) FitPanel(float32)                                                    {}
func (s shotActions) Starting() bool                                                    { return s.starting }
func (s shotActions) StartErr() string                                                  { return s.startErr }
func (shotActions) Shared() string                                                      { return "" }
func (shotActions) Reconnect()                                                          {}
func (shotActions) ChooseFile(string, func(string))                                     {}
func (shotActions) OpenURL(string)                                                      {}
func (shotActions) ChosenLocale() string                                                { return "" }
func (shotActions) SetLocale(string)                                                    {}
func (shotActions) ClearLegacyWrapper(func(string))                                     {}
func (shotActions) RedeemWrapperTicket(string, string, func(appui.WrapperRedeemResult)) {}
func (shotActions) SkipLegacyWrapper()                                                  {}
func (shotActions) CLIStatus() cliinstall.Status {
	return cliinstall.Status{State: cliinstall.StateNotInstalled}
}
func (shotActions) InstallCLI(bool, func(cliinstall.Status, string)) {}
func (shotActions) UninstallCLI(func(cliinstall.Status, string))     {}
func (shotActions) ShareExtensionStatus() shareext.Status {
	return shareext.Status{State: shareext.StateUnavailable}
}
func (shotActions) SetShareExtensionEnabled(bool, func(shareext.Status, string)) {}
func (shotActions) OpenShareExtensionSettings()                                  {}
func (shotActions) FontPackStatus() fontpack.Status {
	return fontpack.Status{State: fontpack.StateUnavailable}
}
func (shotActions) InstallFontPack()     {}
func (shotActions) UninstallFontPack()   {}
func (shotActions) PlexFontsReady() bool { return false }

type setupStage struct {
	name     string
	settings func(*mode.Settings)
	show     mode.Kind
	act      shotActions
	stage    func(v *appui.App, s *setup.Setup, tt *ui.Tester)
}

func standalone(s *mode.Settings) { s.Mode = mode.Standalone }

func typeInto(tt *ui.Tester, placeholder, text string) {
	tt.Frame()
	if tt.Click(placeholder) == nil {
		tt.Type(text)
	}
}

func remoteAddr(s *mode.Settings) { s.RemoteURL = "http://192.168.3.5:18570" }

func nativeStatus(in bool) *client.WrapperStatus {
	w := &client.WrapperStatus{Ready: true, LoggedIn: in, LoginSupported: true}
	if in {
		w.Regions = []string{"us"}
	}
	return w
}

func storage(sv *store.Server) {
	sv.System = &client.SystemInfo{Version: "2.2.2", Storage: []client.Storage{{Name: "downloads_dir", Path: "/Users/someone/Music/AMDL", FreeBytes: 412 << 30, TotalBytes: 994 << 30}}}
}

var setupStages = []setupStage{
	{name: "00-upgrade", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.AppVersion = "v2.6.0"
		v.OpenUpgrade(&mode.LegacyWrapper{
			WrapperAddress:  "http://127.0.0.1:10020",
			HasWrapperToken: true,
			HasWrapperDir:   true,
			Accounts:        []mode.LegacyAccount{{ID: "legacy-1", Name: "someone@icloud.com", Region: "cn"}},
			PrefillEmail:    "someone@icloud.com",
		})
	}},
	{name: "00b-welcome-1", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.AppVersion = "v2.8.0"
		v.Settings.LastSeenVersion = "2.7"
		v.OpenReleaseWelcome(false, true)
	}},
	{name: "00b-welcome-2", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, tt *ui.Tester) {
		v.AppVersion = "v2.8.0"
		v.Settings.LastSeenVersion = "2.7"
		v.OpenReleaseWelcome(false, true)
		tt.Frame()
		_ = tt.Click(locales.UpgradeStepNext())
	}},
	{name: "00b-welcome-3", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, tt *ui.Tester) {
		v.AppVersion = "v2.8.0"
		v.Settings.LastSeenVersion = "2.7"
		v.OpenReleaseWelcome(false, true)
		tt.Frame()
		_ = tt.Click(locales.UpgradeStepNext())
		tt.Frame()
		_ = tt.Click(locales.UpgradeStepNext())
	}},
	{name: "00c-wasm-welcome", settings: remoteAddr, show: mode.Remote, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.AppVersion = "v2.7.0"
		v.BrowserConsole = true
		v.SwitchToClassicConsole = func() {}
		v.OpenWASMConsoleWelcome(true)
	}},
	{name: "01-choose", show: ""},
	{name: "02-local", show: mode.Standalone},
	{name: "10-sign-in", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.Store.Server.Wrapper = nativeStatus(false)
		storage(&v.Store.Server)
	}},
	{name: "10b-signing-in", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, tt *ui.Tester) {
		v.Store.Server.Wrapper = nativeStatus(false)
		storage(&v.Store.Server)
		typeInto(tt, locales.AccountPassword(), "not-a-real-password")
		tt.Key(ui.Shift, ui.KeyTab)
		tt.Type("someone@icloud.com")
		v.Store.Login.Busy, v.Store.Login.Since = true, time.Unix(1_000_000, 0)
		v.Sync()
		tt.Frame()
		tt.Advance(3 * time.Second)
	}},
	{name: "11-code", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.Store.Server.Wrapper = nativeStatus(false)
		v.Store.Login.LoginID = "staged"
		storage(&v.Store.Server)
	}},
	{name: "12-ready", settings: standalone, show: mode.Standalone, stage: func(v *appui.App, _ *setup.Setup, _ *ui.Tester) {
		v.Store.Server.Wrapper = nativeStatus(true)
		v.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "someone@icloud.com", Region: "us", Default: true, Enabled: true, State: client.AccountActive}}
		storage(&v.Store.Server)
	}},
	{name: "15-remote", settings: remoteAddr, show: mode.Remote, stage: func(_ *appui.App, s *setup.Setup, _ *ui.Tester) {
		s.Server = setup.Server{Address: "http://192.168.3.5:18570", State: setup.Ready,
			Reach:   setup.Line{State: setup.Ready, Text: "amdl 2.2.2 · 38 ms"},
			Account: setup.Line{State: setup.Ready, Text: "us, cn"},
			Folder:  setup.Line{State: setup.Ready, Text: "/volume1/music · 2.1 TB free"}}
	}},
}

func stagedSetup(post func(func())) *setup.Setup {
	return setup.New(post, setup.Deps{})
}

func renderSetupShots(dir string, dirs mode.Dirs, only shotFilter, fastShaders bool) (int, error) {
	post := func(fn func()) { fn() }
	wrote := 0
	for _, st := range setupStages {
		for _, theme := range []string{"dark", "light"} {
			for _, size := range [][2]int{{1280, 800}, {820, 560}} {
				name := fmt.Sprintf("setup-%s-%s-%d", st.name, theme, size[0])
				if !only.match(name) {
					continue
				}
				settings := mode.DefaultSettings()
				if st.settings != nil {
					st.settings(&settings)
				}
				s := stagedSetup(post)
				v := &appui.App{Store: store.New(post, nil), Art: artwork.New(post), Settings: settings, Dirs: dirs,
					Act: st.act, Theme: theme, Setup: s, NoMotion: true, FlatBackdrop: true}
				v.OpenSetup(st.show)
				tt := ui.NewTester(v.View, float32(size[0]), float32(size[1]))
				tt.SetLocale(locales.Current())
				tt.SetScale(2)
				tt.Frame()
				if st.stage != nil {
					st.stage(v, s, tt)
					v.Sync()
				}
				if !fastShaders {
					v.FlatBackdrop = false
					v.Sync()
				}
				tt.Frame()
				path := filepath.Join(dir, name+".png")
				if err := writePNG(path, tt.Image()); err != nil {
					return wrote, err
				}
				fmt.Println("wrote", path)
				wrote++
			}
		}
	}
	for _, theme := range []string{"dark", "light"} {
		for _, kind := range []string{"remote", "standalone"} {
			name := fmt.Sprintf("connection-%s-%s", kind, theme)
			if !only.match(name) {
				continue
			}
			settings := mode.DefaultSettings()
			settings.Mode, settings.RemoteURL = mode.Standalone, "http://192.168.3.5:18570"
			if kind == "remote" {
				settings.Mode = mode.Remote
			}
			v := &appui.App{Store: store.New(post, nil), Art: artwork.New(post), Settings: settings, Dirs: dirs,
				Act: shotActions{}, Theme: theme, Setup: stagedSetup(post), NoMotion: true, FlatBackdrop: fastShaders}
			v.Store.Server.Wrapper = nativeStatus(true)
			v.GoSettings("connection")
			tt := ui.NewTester(v.View, 1280, 800)
			tt.SetLocale(locales.Current())
			tt.SetScale(2)
			tt.Frame()
			path := filepath.Join(dir, name+".png")
			if err := writePNG(path, tt.Image()); err != nil {
				return wrote, err
			}
			fmt.Println("wrote", path)
			wrote++
		}
	}
	seen := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, theme := range []string{"dark", "light"} {
		for _, kind := range []string{"accounts", "none"} {
			name := fmt.Sprintf("account-%s-%s", kind, theme)
			if !only.match(name) {
				continue
			}
			settings := mode.DefaultSettings()
			settings.Mode = mode.Standalone
			v := &appui.App{Store: store.New(post, nil), Art: artwork.New(post), Settings: settings, Dirs: dirs,
				Act: shotActions{}, Theme: theme, Setup: stagedSetup(post), NoMotion: true, FlatBackdrop: true}
			sv := &v.Store.Server
			sv.Read = seen
			sv.Wrapper = nativeStatus(kind == "accounts")
			sv.Accounts = []client.Account{}
			if kind == "accounts" {
				sv.Wrapper.Regions = []string{"cn", "us"}
				sv.Accounts = []client.Account{
					{ID: "a1", Name: "someone@icloud.com", Region: "cn", Default: true, Enabled: true, LibrarySync: true, AppleLibrary: true, State: client.AccountActive, AddedAt: seen, SeenAt: &seen},
					{ID: "a2", Name: "someone.us@icloud.com", Region: "us", Position: 1, Enabled: true, State: client.AccountActive, AddedAt: seen, SeenAt: &seen},
				}
			}
			v.Store.Config.Values = map[string]any{"catalog": map[string]any{"default_storefront": "cn", "language": ""}}
			v.GoSettings("account")
			tt := ui.NewTester(v.View, 1280, 800)
			tt.SetLocale(locales.Current())
			tt.SetScale(2)
			tt.Frame()
			if !fastShaders {
				v.FlatBackdrop = false
				v.Sync()
			}
			tt.Frame()
			path := filepath.Join(dir, name+".png")
			if err := writePNG(path, tt.Image()); err != nil {
				return wrote, err
			}
			fmt.Println("wrote", path)
			wrote++
		}
	}
	return wrote, nil
}
